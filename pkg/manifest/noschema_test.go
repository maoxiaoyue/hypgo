package manifest

import (
	"strings"
	"testing"

	hypcontext "github.com/maoxiaoyue/hypgo/pkg/context"
	"github.com/maoxiaoyue/hypgo/pkg/router"
	"github.com/maoxiaoyue/hypgo/pkg/schema"
)

// TestLintNoSchemaRoutes：router.NoSchema 宣告的路由不回報 no_schema、不算進 Total，列在 Exempt；
// 對不上的宣告（路由不存在、或已經有 Schema）回報資訊級的 stale_no_schema
func TestLintNoSchemaRoutes(t *testing.T) {
	h := func(c *hypcontext.Context) {}
	type out struct{ OK bool }
	r := router.New()
	schema.Global().Reset()
	t.Cleanup(schema.Global().Reset)
	reg := schema.Global()
	reg.Register(schema.Route{Method: "GET", Path: "/api/a", Summary: "a", Output: out{}})
	r.GET("/api/a", h)
	r.POST("/webhooks/stripe", h)
	r.POST("/webhooks/other", h)

	r.NoSchema("post", "/webhooks/stripe", " signed by Stripe ")
	r.NoSchema("GET", "/api/a", "has a schema now")
	r.NoSchema("GET", "/gone", "removed")

	rep := lintRoutes(r, reg)
	if rep.Total != 2 || rep.WithSchema != 1 || rep.Coverage != "1/2" {
		t.Errorf("coverage = %s (total %d, with schema %d), want 1/2", rep.Coverage, rep.Total, rep.WithSchema)
	}
	if len(rep.Exempt) != 1 || rep.Exempt[0].Route != "POST /webhooks/stripe" || rep.Exempt[0].Reason != "signed by Stripe" {
		t.Errorf("exempt = %+v", rep.Exempt)
	}
	kinds := map[string]string{}
	for _, w := range rep.Warnings {
		kinds[w.Route] = w.Kind
	}
	want := map[string]string{
		"POST /webhooks/other": "no_schema",
		"GET /api/a":           "stale_no_schema",
		"GET /gone":            "stale_no_schema",
	}
	for route, kind := range want {
		if kinds[route] != kind {
			t.Errorf("%s: kind = %q, want %q (all: %v)", route, kinds[route], kind, kinds)
		}
	}
	if _, reported := kinds["POST /webhooks/stripe"]; reported {
		t.Error("the exempt route was reported")
	}
	if !InfoKind("stale_no_schema") {
		t.Error("stale_no_schema should be info level")
	}
	if text := FormatLint(rep); !strings.Contains(text, "已排除 1 條") {
		t.Errorf("report does not mention the exemption:\n%s", text)
	}
}

// TestLintNoSchemaGroupAndAny：Group.NoSchema 的路徑相對於 Group；"ANY" 涵蓋 r.Any 註冊的所有方法。
// 先前只有 Router 版本、路徑要寫完整前綴，NoSchema("ANY", …) 只會產生 stale_no_schema
func TestLintNoSchemaGroupAndAny(t *testing.T) {
	h := func(c *hypcontext.Context) {}
	r := router.New()
	schema.Global().Reset()
	t.Cleanup(schema.Global().Reset)

	hooks := r.NewGroup("/hooks")
	hooks.POST("/stripe", h)
	hooks.NoSchema("POST", "/stripe", "signed")
	r.Any("/proxy", h)
	r.NoSchema("any", "/proxy", "passes through")
	r.Static("/static", t.TempDir())

	rep := lintRoutes(r, schema.Global())
	if rep.Total != 0 || len(rep.Warnings) != 0 {
		t.Errorf("total = %d, warnings = %+v", rep.Total, rep.Warnings)
	}
	// GET / POST / PUT / PATCH / DELETE（HEAD 與 OPTIONS 本來就不檢查）加上 /hooks/stripe
	if len(rep.Exempt) != 6 {
		t.Errorf("exempt = %+v", rep.Exempt)
	}
	if rep.StaticRoutes == 0 {
		t.Error("static routes should be counted so hyp lint can tell them from an empty project")
	}
}
