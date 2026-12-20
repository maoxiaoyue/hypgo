// Package third 是 2026-12-19 問題清單的迴歸測試夾具，預期結果見路由註解與 problems1219_test.go。
package third

import (
	hypcontext "github.com/maoxiaoyue/hypgo/pkg/context"
	"github.com/maoxiaoyue/hypgo/pkg/router"
	"github.com/maoxiaoyue/hypgo/pkg/schema"
)

type Req struct{ A string }
type Other struct{ B string }

type Hook interface{ Run(c *hypcontext.Context) }

var hook Hook

func noBind(c *hypcontext.Context) { c.String(200, "x") }

// 兩個 return：實際回傳哪一個要看參數
func pick(legacy bool) hypcontext.HandlerFunc {
	if !legacy {
		return func(c *hypcontext.Context) { var r Req; c.BindInput(&r) }
	}
	return func(c *hypcontext.Context) { var o Other; c.BindInput(&o) }
}

// 巢狀閉包裡的 return 不算第二個
func nested() hypcontext.HandlerFunc {
	return func(c *hypcontext.Context) {
		var r Req
		if !c.BindInput(&r) {
			return
		}
	}
}

// 閉包先存進變數
func bindVar() hypcontext.HandlerFunc {
	h := func(c *hypcontext.Context) { var r Req; c.BindInput(&r) }
	return h
}

// 回傳具名函式
func named() hypcontext.HandlerFunc { return noBind }

// 回傳自己的呼叫結果：不能追不完
func loop() hypcontext.HandlerFunc { return loop() }

// 中間件與 handler 共用的 helper，裡面有追不到的呼叫
func shared(c *hypcontext.Context)    { hook.Run(c) }
func mw(c *hypcontext.Context)        { shared(c); c.Next() }
func viaShared(c *hypcontext.Context) { shared(c) }

// Register 每條路由的預期結果見註解
func Register(r *router.Router) {
	r.Schema(schema.Route{Method: "POST", Path: "/pick", Input: Req{}}).Handle(pick(false))              // skipped
	r.Schema(schema.Route{Method: "POST", Path: "/pick-first", Input: Req{}}).Handle(pick(true), noBind) // skipped
	r.Schema(schema.Route{Method: "POST", Path: "/nested", Input: Req{}}).Handle(nested())               // 通過
	r.Schema(schema.Route{Method: "POST", Path: "/bind-var", Input: Req{}}).Handle(bindVar(), noBind)    // skipped
	r.Schema(schema.Route{Method: "GET", Path: "/bind-var-get", Input: Req{}}).Handle(bindVar(), noBind) // unverified
	r.Schema(schema.Route{Method: "POST", Path: "/named", Input: Req{}}).Handle(named(), noBind)         // no_bindinput，沒有附註
	r.Schema(schema.Route{Method: "POST", Path: "/loop", Input: Req{}}).Handle(loop())                   // skipped
	r.Schema(schema.Route{Method: "POST", Path: "/shared", Input: Req{}}).Handle(mw, viaShared)          // skipped
	r.Schema(schema.Route{Method: "POST", Path: "/hook-first", Input: Req{}}).Handle(mw, noBind)         // no_bindinput，附註
}
