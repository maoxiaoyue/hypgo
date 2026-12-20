package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/maoxiaoyue/hypgo/pkg/lintdeep"
	"github.com/maoxiaoyue/hypgo/pkg/manifest"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var lintCmd = &cobra.Command{
	Use:   "lint [packages]",
	Short: "Check Schema completeness (manifest) and Schema↔handler alignment (--deep)",
	Long: `Check Schema completeness using the lint section of the project manifest,
and optionally run a static (compile-time) Schema↔handler alignment check.

SHALLOW (default) — runs the project to collect its current routes (the same
way as hyp context: the main package is built and run with HYPGO_MANIFEST_OUT;
server.Start() writes the manifest to a temporary file and returns without
listening) and reports declaration-level gaps:
  no_schema            Route registered without r.Schema(...)
  missing_input        POST/PUT/PATCH with a Schema but no Input declared
                       (set NoInput: true when there is no request body)
  missing_output       Non-DELETE with a Schema but no Output declared
                       (declare a 204 in Responses when nothing is returned)
  missing_dive         Input has a slice / map of structs with validate rules but
                       no dive, so the elements are never validated
  invalid_validate_tag A validate tag that cannot be used (a mistyped rule):
                       requests to that route would answer 500
  config_warning       An unknown key in the config files (see pkg/config)
  missing_summary      Schema present but Summary empty (info level)
  unregistered_schema  Schema registered but the router has no such route (info level)
  stale_no_schema      A router.NoSchema declaration that matches no schema-less
                       route any more (info level)

A route that has no Schema on purpose (a webhook whose body is verified by the
sender's signature, a third-party handler) is declared in code with
  r.NoSchema("POST", "/webhooks/stripe", "reason")
It is then not reported, not counted in the coverage, and listed with its reason
in the manifest's lint.exempt.

When there are no REST routes to check, nothing is marked as passing: the report
says so. A project that registered no routes at all fails the check, with or
without --strict (a dropped routers.Setup call looks exactly like that); one that
only serves static files does not.

Running the project means main() runs up to server.Start(): it has to get there
without a database or other services, and whatever it does on the way (opening
its log file, for instance) happens. A program that is still running after
--timeout (default 1m) is stopped and the check fails; that is what a gRPC
project does, since it never calls server.Start(). Use --no-refresh for those.
CLI / Desktop projects run ./tools/genctx instead; a genctx generated before
v0.9.3 rewrites .hyp/context.yaml.

With --no-refresh (or -f) the check reads an existing manifest file instead of
running the project. That file is only as fresh as the last server start or
hyp context run: routes added since then are not seen, and a warning is printed
when a .go file is newer than it. -p and --timeout have no meaning there and are
rejected.

DEEP (--deep) — statically analyzes Go source (go/types), no running server or
traffic required. For every route registered with r.Schema(...).Handle(h) or
RegisterSchema it checks the handler (and helpers it passes c to) binds the
declared Input via c.BindInput:
  deep:input_mismatch  handler binds a type different from the declared Input
  deep:no_bindinput    writable handler never calls c.BindInput at all
  deep:input_unbound   GET / DELETE handler with a declared Input never calls
                       c.BindInput (info level: only fails with --strict)
Every handler passed to Handle(...) is scanned, so the binding may live in an
earlier one. Positions are relative to the module root.
This promotes the "bound wrong struct" silent failure — previously only the
runtime BindInput reporter could catch it (and only when a request fired) — into
a build-time CI gate. Routes that cannot be resolved statically are listed as
skipped (never silently counted as passing).

Exit codes:
  0   no actionable warnings
  1   one or more warnings (info-level ones only fail with --strict); the project
      registered no routes at all; the project could not be run to collect its routes;
      any deep finding or package load error (compile errors, patterns matching
      nothing); skipped routes with --strict; a manifest with no lint section;
      a manifest named with -f that cannot be read; package arguments without --deep

Paths: the manifest and the default ./... scan are relative to the module root
(nearest go.mod going up), so the result doesn't depend on the current directory.
A -f path and package patterns are relative to the current directory.

Flags:
  -f, --file     Read this manifest file instead of running the project
  --no-refresh   Read .hyp/context.yaml instead of running the project
  -p, --pkg      Main package to run (default: .)
  --timeout      How long the project may run before it is stopped (default: 1m)
  --deep         Also run the static source-level Schema↔handler check
  --strict       Also fail on info-level findings and skipped routes
  --quiet        Print only the shallow coverage summary line
  --json         Print the whole result as one JSON object on stdout (for CI
                 annotations); the exit code is unchanged

Examples:
  hyp lint                      Run the project and check its routes
  hyp lint --no-refresh         Check the existing .hyp/context.yaml
  hyp lint --deep               Shallow + deep (deep scans the whole module)
  hyp lint --deep ./pkg/api/... Deep check restricted to a package pattern
  hyp lint --deep --strict      Also fail when any route could not be verified`,
	RunE:          runLint,
	SilenceUsage:  true,
	SilenceErrors: false,
}

func init() {
	lintCmd.Flags().StringP("file", "f", ".hyp/context.yaml", "Read this manifest file instead of running the project")
	lintCmd.Flags().Bool("no-refresh", false, "Read .hyp/context.yaml instead of running the project")
	lintCmd.Flags().StringP("pkg", "p", ".", "Main package to run")
	lintCmd.Flags().Duration("timeout", defaultCollectTimeout, "How long the project may run before it is stopped (compilation not included)")
	lintCmd.Flags().Bool("deep", false, "Run static (compile-time) Schema↔handler alignment check")
	lintCmd.Flags().Bool("strict", false, "Also fail on info-level findings and routes --deep could not verify")
	lintCmd.Flags().Bool("quiet", false, "Print only the coverage summary line")
	lintCmd.Flags().Bool("json", false, "Print the result as one JSON object on stdout")
}

// lintResult 是 --json 的輸出；文字報告也由它產生
type lintResult struct {
	Source     string `json:"source"`          // "project" 或 manifest 檔路徑；淺層檢查被略過時為空
	Stale      string `json:"stale,omitempty"` // 比 manifest 新的 .go 檔（只在讀檔時）
	Coverage   string `json:"coverage,omitempty"`
	Total      int    `json:"total"`
	WithSchema int    `json:"with_schema"`
	Routes     int    `json:"routes"`          // manifest 裡的路由總數（含非 REST 與忽略清單裡的）
	NonREST    int    `json:"non_rest_routes"` // 其中非 REST 協議的
	// StaticRoutes 靜態檔案路由的數量（不在 Routes 裡）
	StaticRoutes int                   `json:"static_routes,omitempty"`
	Warnings     []lintJSONWarning     `json:"warnings"`
	Exempt       []manifest.LintExempt `json:"exempt,omitempty"`
	Deep         *lintJSONDeep         `json:"deep,omitempty"`
	Failures     int                   `json:"failures"`
	OK           bool                  `json:"ok"`
}

type lintJSONWarning struct {
	Route   string `json:"route"`
	Kind    string `json:"kind"`
	Level   string `json:"level"` // "warning" 或 "info"
	Message string `json:"message"`
}

type lintJSONDeep struct {
	Analyzed   int               `json:"analyzed"`
	Findings   []lintJSONFinding `json:"findings"`
	Info       []lintJSONFinding `json:"info"`
	Skipped    []lintJSONFinding `json:"skipped"`
	LoadErrors []string          `json:"load_errors"`
	// Unverified 讀取類路由（GET / DELETE…）的 handler 把 c 傳給追不到的函式：無法判定，也不算失敗
	Unverified int `json:"unverified,omitempty"`
}

type lintJSONFinding struct {
	Route   string `json:"route"`
	Kind    string `json:"kind,omitempty"`
	Message string `json:"message"`
	Pos     string `json:"pos,omitempty"`
}

func runLint(cmd *cobra.Command, args []string) error {
	file, _ := cmd.Flags().GetString("file")
	deep, _ := cmd.Flags().GetBool("deep")
	strict, _ := cmd.Flags().GetBool("strict")
	quiet, _ := cmd.Flags().GetBool("quiet")
	asJSON, _ := cmd.Flags().GetBool("json")

	// 先前未帶 --deep 時套件參數被靜默忽略，使用者以為只檢查了指定套件
	if len(args) > 0 && !deep {
		return fmt.Errorf("package arguments (%v) are only used by --deep; the shallow check always reads the whole manifest", args)
	}

	noRefresh, _ := cmd.Flags().GetBool("no-refresh")
	pkg, _ := cmd.Flags().GetString("pkg")
	explicitFile := cmd.Flags().Changed("file")
	readsFile := explicitFile || noRefresh
	// 讀檔時不執行專案，-p / --timeout 沒有作用。先前靜默忽略：-p ./nope --timeout 1ns 照樣通過
	if readsFile {
		for _, name := range []string{"pkg", "timeout"} {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s only applies when hyp lint runs the project; it has no effect with --no-refresh / -f", name)
			}
		}
	}

	// 預設路徑以專案根目錄為準：先前在子目錄執行 --deep 只分析該子目錄並 exit 0
	root := moduleRoot(".")
	if !explicitFile {
		file = filepath.Join(root, file)
	}

	res := &lintResult{Warnings: []lintJSONWarning{}}
	say := func(format string, a ...interface{}) {
		if !asJSON {
			fmt.Printf(format, a...)
		}
	}

	// ── 淺層（manifest）檢查 ──
	// 預設實際執行專案取得目前的路由。先前只讀磁碟上的 .hyp/context.yaml：它只在 server 啟動或
	// hyp context 時更新，新增一條沒有 Schema 的路由後沒重跑，CI 用的是舊檔而照樣通過
	var m *manifest.Manifest
	if !readsFile {
		// 先前不在 Go module 內時把 go 工具的錯誤原樣印出來
		if _, err := requireModuleRoot(); err != nil {
			return fmt.Errorf("%w; hyp lint runs the project to collect its routes (--no-refresh / -f read a manifest file instead)", err)
		}
		collected, cerr := collectManifest(cmd, root, pkg)
		if cerr != nil {
			return fmt.Errorf("cannot collect the project's routes: %w\n  hint: -p <pkg> selects the main package; --no-refresh checks the existing %s instead", cerr, file)
		}
		m, res.Source = collected, "project"
		if m.Lint == nil {
			return lintSectionMissing("the manifest collected from the project")
		}
	} else if data, err := os.ReadFile(file); err != nil {
		// 明確指定的 -f 讀不到一定是打錯：先前帶 --deep 時只印一行就略過
		if !deep || explicitFile {
			return fmt.Errorf("cannot read manifest %q: %w\n  hint: start the server once so AutoSync writes %s, or run `hyp context -o %s`", file, err, file, file)
		}
		say("（略過 manifest 淺層檢查：無法讀取 %s；改以 --deep 直接分析原始碼）\n", file)
	} else {
		// yaml.Unmarshal 同時可解析 JSON（YAML 為 JSON 超集）
		var parsed manifest.Manifest
		if err := yaml.Unmarshal(data, &parsed); err != nil {
			return fmt.Errorf("invalid manifest %q: %w", file, err)
		}
		if parsed.Lint == nil {
			return lintSectionMissing(fmt.Sprintf("manifest %q", file))
		}
		m, res.Source = &parsed, filepath.ToSlash(file)
		// 讀檔的結果只跟上次產生時一樣新。先前過期的檔案照樣印 ✓，沒有任何提示
		if newer := newerGoFile(root, file); newer != "" {
			res.Stale = newer
			fmt.Fprintf(os.Stderr, "⚠ %s is older than %s: routes changed since then are not checked. Run hyp lint without --no-refresh / -f to check the current code.\n", showPath(file), newer)
		}
	}

	if m != nil {
		res.Failures += shallowReport(m, res, strict, quiet, say)
	}

	// ── 深層（原始碼）檢查 ──
	if deep {
		dir := root
		if len(args) > 0 {
			dir = "." // 使用者給的套件樣式相對於當前目錄
		}
		rep, derr := lintdeep.AnalyzeFrom(root, dir, args...)
		if derr != nil {
			return fmt.Errorf("deep analyze failed: %w", derr)
		}
		say("\n%s\n", lintdeep.Format(rep))
		res.Deep = deepJSON(rep)
		// 載入錯誤代表分析不完整：先前只有 --strict 才算失敗，打錯樣式或編譯不過都會通過
		res.Failures += len(rep.Findings) + len(rep.LoadErrors)
		if strict {
			res.Failures += len(rep.Skipped) + len(rep.Info)
		}
	}

	res.OK = res.Failures == 0
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return err
		}
	}
	if res.Failures > 0 {
		return fmt.Errorf("schema lint failed: %d issue(s)", res.Failures)
	}
	return nil
}

// lintSectionMissing：先前印「Nothing to check」並 exit 0，manifest 過舊或不完整時 CI gate 靜默通過
func lintSectionMissing(source string) error {
	return fmt.Errorf("%s has no lint section (generated by an older hypgo, or not by AutoSync); regenerate it with `hyp context -o .hyp/context.yaml` or by starting the server once", source)
}

// shallowReport 把 manifest 的 lint 區段填進 res 並印出文字報告，回傳要算成失敗的數量
// （資訊級的警告僅 --strict 計入）
func shallowReport(m *manifest.Manifest, res *lintResult, strict, quiet bool, say func(string, ...interface{})) int {
	lint := m.Lint
	res.Coverage, res.Total, res.WithSchema, res.Exempt = lint.Coverage, lint.Total, lint.WithSchema, lint.Exempt
	res.Routes = len(m.Routes)
	for _, r := range m.Routes {
		if r.Protocol != "" {
			res.NonREST++
		}
	}
	hard, info := 0, 0
	for _, w := range lint.Warnings {
		level := "warning"
		if manifest.InfoKind(w.Kind) {
			level = "info"
			info++
		} else {
			hard++
		}
		res.Warnings = append(res.Warnings, lintJSONWarning{Route: w.Route, Kind: w.Kind, Level: level, Message: w.Message})
	}

	// 沒有可檢查的 REST 路由時不標成通過。先前印「✓ 所有可檢查路由皆已宣告完整 Schema」與 0/0：
	// main() 漏掉 routers.Setup 的專案，CI gate 照樣是綠的
	nothing := lint.Total == 0 && len(lint.Warnings) == 0
	failures := hard
	if strict {
		failures += info
	}
	// 一條路由都沒有就是失敗。先前只有 --strict 才算，而 --strict 同時讓所有資訊級發現失敗，
	// 無法單獨開啟；--json 也沒有對應的項目，回的是 "ok": true。
	// 只提供靜態檔案的專案不算（靜態路由不列在 manifest 的 routes）
	res.StaticRoutes = lint.StaticRoutes
	if nothing && res.Routes == 0 && lint.StaticRoutes == 0 {
		failures++
		res.Warnings = append(res.Warnings, lintJSONWarning{Kind: "no_routes", Level: "warning",
			Message: "the project registered no routes: nothing was checked (does main() call the route registration function?)"})
	}

	switch {
	case quiet && nothing:
		say("Schema coverage: %s (nothing to check: %s)\n", lint.Coverage, nothingReason(res, false))
	case quiet:
		// 先前只寫 "N warning(s)"，把資訊級也算進去，與結尾的 "N issue(s)" 對不上
		say("Schema coverage: %s (%d warning(s), %d info)\n", lint.Coverage, hard, info)
	case nothing:
		say("Schema 完整度檢查\n─────────────────────────────────────────────\n%s\nSchema 覆蓋率：%s\n", nothingReason(res, true), lint.Coverage)
	default:
		say("%s\n", manifest.FormatLint(lint))
	}
	return failures
}

// nothingReason 說明為什麼沒有路由可以檢查
func nothingReason(res *lintResult, zh bool) string {
	rest := res.Routes - res.NonREST
	switch {
	case res.Routes == 0 && res.StaticRoutes > 0 && zh:
		return fmt.Sprintf("○ 沒有需要檢查的 REST 路由：只有 %d 條靜態檔案路由", res.StaticRoutes)
	case res.Routes == 0 && res.StaticRoutes > 0:
		return fmt.Sprintf("only %d static file route(s)", res.StaticRoutes)
	case res.Routes == 0 && zh:
		return "⚠ [no_routes] 專案沒有註冊任何路由：沒有東西可以檢查，視為失敗（main() 有呼叫路由註冊函式嗎？）"
	case res.Routes == 0:
		return "no_routes: the project registered no routes"
	case zh:
		return fmt.Sprintf("○ 沒有需要檢查的 REST 路由：%d 條非 REST 協議的路由不在檢查範圍，%d 條 REST 路由在忽略清單或已用 NoSchema 排除", res.NonREST, rest)
	}
	return fmt.Sprintf("%d non-REST route(s) are out of scope, %d REST route(s) are ignored or exempt", res.NonREST, rest)
}

// deepJSON 把深層檢查的結果轉成 --json 的形狀
func deepJSON(rep *lintdeep.Report) *lintJSONDeep {
	out := &lintJSONDeep{Analyzed: rep.Analyzed, Findings: []lintJSONFinding{}, Info: []lintJSONFinding{},
		Skipped: []lintJSONFinding{}, LoadErrors: append([]string{}, rep.LoadErrors...)}
	for _, f := range rep.Findings {
		out.Findings = append(out.Findings, lintJSONFinding{Route: f.Route, Kind: f.Kind, Message: f.Message, Pos: f.Pos})
	}
	for _, f := range rep.Info {
		out.Info = append(out.Info, lintJSONFinding{Route: f.Route, Kind: f.Kind, Message: f.Message, Pos: f.Pos})
	}
	for _, sk := range rep.Skipped {
		out.Skipped = append(out.Skipped, lintJSONFinding{Route: sk.Route, Message: sk.Reason, Pos: sk.Pos})
	}
	out.Unverified = rep.Unverified
	return out
}
