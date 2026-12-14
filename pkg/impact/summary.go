package impact

import (
	"fmt"
	"sort"
	"strings"
)

// Summary 是多個檔案的報告合併後的摘要（hyp impact a.go b.go）。
// 先前一次只能分析一個檔案；一個 PR 通常改好幾個檔案，要自己把各份報告的路由與測試加起來
type Summary struct {
	Risk  string        `json:"risk"`  // 各檔案中最高的風險等級
	Files []SummaryFile `json:"files"` // 依風險由高到低
	// Routes 是與這些檔案有關的路由的聯集（direct / possible / uses）；同一條路由取關係最近的那一筆
	Routes []RouteImpact `json:"routes,omitempty"`
	// PackageRoutes 是只落在受影響套件裡、沒有引用這些檔案的路由數（不在 Routes 裡）
	PackageRoutes    int      `json:"package_routes"`
	RoutesKnown      bool     `json:"routes_known"`
	Tests            int      `json:"tests"`                       // 受影響的測試數（各套件只算一次）
	UntestedPackages []string `json:"untested_packages,omitempty"` // 受影響但沒有測試的套件
	TestCommand      string   `json:"test_command,omitempty"`      // 合併後的 go test 指令
	NextSteps        []string `json:"next_steps,omitempty"`
	// Skipped 給了但不存在的檔案（分支上刪除的檔案）：沒有報告
	Skipped []string `json:"skipped,omitempty"`
}

// SummaryFile 一個檔案的風險等級
type SummaryFile struct {
	Target string `json:"target"`
	Risk   string `json:"risk"`
}

// riskRank 風險等級的順序；不認得的等級回 -1
func riskRank(risk string) int {
	switch strings.ToUpper(strings.TrimSpace(risk)) {
	case "NONE":
		return 0
	case "LOW":
		return 1
	case "MEDIUM":
		return 2
	case "HIGH":
		return 3
	}
	return -1
}

// RiskAtLeast 回報 risk 是否達到 threshold（NONE < LOW < MEDIUM < HIGH，不分大小寫）；
// 任一個不是認得的等級時回 false
func RiskAtLeast(risk, threshold string) bool {
	r, t := riskRank(risk), riskRank(threshold)
	return r >= 0 && t >= 0 && r >= t
}

// Summarize 合併多份報告
func Summarize(reports []*ImpactReport) *Summary {
	s := &Summary{Risk: "NONE"}
	viaRank := map[string]int{ViaDirect: 0, ViaPossible: 1, ViaUses: 2, ViaPackage: 3}
	routes := map[string]RouteImpact{}
	tests := map[string]int{}
	untested := map[string]bool{}
	testPaths := map[string]bool{}
	seenStep := map[string]bool{}

	for _, r := range reports {
		s.Files = append(s.Files, SummaryFile{Target: r.Target, Risk: r.Risk})
		if riskRank(r.Risk) > riskRank(s.Risk) {
			s.Risk = r.Risk
		}
		s.RoutesKnown = s.RoutesKnown || r.RoutesKnown
		for _, route := range r.Routes {
			if prev, ok := routes[route.Route]; !ok || viaRank[route.Via] < viaRank[prev.Via] {
				routes[route.Route] = route
			}
		}
		for _, t := range r.Tests {
			tests[t.File] = t.TestCount
		}
		for _, pkg := range r.UntestedPackages {
			untested[pkg] = true
		}
		for _, p := range strings.Fields(strings.TrimPrefix(r.TestCommand, "go test")) {
			testPaths[p] = true
		}
		for _, step := range r.NextSteps {
			if step == r.TestCommand || seenStep[step] {
				continue // 各檔案自己的 go test 指令由合併後的那一個取代
			}
			seenStep[step] = true
			s.NextSteps = append(s.NextSteps, step)
		}
	}

	for _, route := range routes {
		if route.Via == ViaPackage {
			s.PackageRoutes++
			continue
		}
		s.Routes = append(s.Routes, route)
	}
	sort.Slice(s.Routes, func(i, j int) bool {
		if viaRank[s.Routes[i].Via] != viaRank[s.Routes[j].Via] {
			return viaRank[s.Routes[i].Via] < viaRank[s.Routes[j].Via]
		}
		return s.Routes[i].Route < s.Routes[j].Route
	})
	sort.SliceStable(s.Files, func(i, j int) bool { return riskRank(s.Files[i].Risk) > riskRank(s.Files[j].Risk) })
	for _, n := range tests {
		s.Tests += n
	}
	s.UntestedPackages = sortedKeys(untested)
	if len(testPaths) > 0 {
		s.TestCommand = "go test " + strings.Join(sortedKeys(testPaths), " ")
		s.NextSteps = append([]string{s.TestCommand}, s.NextSteps...)
	}
	return s
}

// FormatSummary 輸出合併摘要（接在各檔案的報告之後）
func FormatSummary(s *Summary) string {
	var sb strings.Builder
	if len(s.Files) == 1 {
		sb.WriteString("Combined (1 file)\n")
	} else {
		fmt.Fprintf(&sb, "Combined (%d files)\n", len(s.Files))
	}
	fmt.Fprintf(&sb, "Highest risk: %s\n", s.Risk)
	for _, f := range s.Files {
		fmt.Fprintf(&sb, "  %-6s %s\n", f.Risk, f.Target)
	}
	for _, f := range s.Skipped {
		fmt.Fprintf(&sb, "  %-6s %s (not found: deleted? what depended on it is not analysed)\n", "-", f)
	}
	sb.WriteString("\n")

	switch {
	case !s.RoutesKnown:
		sb.WriteString("Routes: unknown (no .hyp/context.yaml; run hyp context)\n")
	case len(s.Routes) == 0 && s.PackageRoutes == 0:
		sb.WriteString("Routes: none affected\n")
	default:
		fmt.Fprintf(&sb, "Routes related to these files (%d):\n", len(s.Routes))
		for i, route := range s.Routes {
			if i == reportListLimit {
				fmt.Fprintf(&sb, "  ... and %d more\n", len(s.Routes)-i)
				break
			}
			fmt.Fprintf(&sb, "  → %s  (%s)\n", route.Route, route.Via)
		}
		if s.PackageRoutes > 0 {
			fmt.Fprintf(&sb, "  %d more route(s) are only in affected packages\n", s.PackageRoutes)
		}
	}
	sb.WriteString("\n")

	fmt.Fprintf(&sb, "Affected tests: %d\n", s.Tests)
	if len(s.UntestedPackages) > 0 {
		fmt.Fprintf(&sb, "Affected packages without tests: %s\n", limitList(s.UntestedPackages, reportListLimit))
	}
	if len(s.NextSteps) > 0 {
		sb.WriteString("\nNext steps:\n")
		for _, step := range s.NextSteps {
			fmt.Fprintf(&sb, "  %s\n", step)
		}
	}
	return sb.String()
}
