package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// runHyp 以 rootCmd 執行一次 hyp 命令；panic 轉為 error，執行後把所有旗標恢復預設值
func runHyp(t *testing.T, args ...string) (err error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		resetFlags(rootCmd)
	}()
	rootCmd.SetArgs(args)
	return rootCmd.Execute()
}

func resetFlags(c *cobra.Command) {
	reset := func(f *pflag.Flag) {
		if f.Changed {
			f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
	c.Flags().VisitAll(reset)
	c.PersistentFlags().VisitAll(reset)
	for _, sub := range c.Commands() {
		resetFlags(sub)
	}
}

// offlineGo 讓 hyp new / hyp api 找不到 go 與 git：略過 go get @latest（不連網、不受 module cache 影響）
func offlineGo(t *testing.T) {
	t.Setenv("PATH", "")
}

// TestRunRestartRegisteredDockerRemoved 迴歸測試（A1）：run / restart 註冊的是真正的實作，docker 已移除。
// 歷史 bug：main.go 註冊了空的 Run stub，hyp run / restart / docker 什麼都不做就 exit 0
func TestRunRestartRegisteredDockerRemoved(t *testing.T) {
	found := map[string]*cobra.Command{}
	for _, c := range rootCmd.Commands() {
		found[c.Name()] = c
	}
	for _, name := range []string{"run", "restart"} {
		c := found[name]
		if c == nil || c.RunE == nil {
			t.Errorf("hyp %s is not wired to an implementation (cmd=%v)", name, c)
		}
	}
	if c := found["docker"]; c != nil {
		t.Errorf("hyp docker should be removed, still registered: %q", c.Short)
	}
}

// TestRestartFailsWithoutPIDFile 迴歸測試（A1）：沒有 hypgo.pid（或在 Windows 上）時 restart 回錯。
// 歷史 bug：Unix 上改以 pgrep -f main.go 找行程並送 SIGUSR2（會殺掉編輯器等無關行程）；Windows 印訊息後 exit 0
func TestRestartFailsWithoutPIDFile(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := runHyp(t, "restart"); err == nil {
		t.Fatal("hyp restart should fail without hypgo.pid / on Windows")
	}
}

// TestRunDevRestartsOnChange 迴歸測試（A1）：hyp run 改檔後重建並重啟，舊行程結束、埠被釋放。
// 歷史 bug：以 go run 啟動並送 SIGTERM——Windows 不支援（cmd.Wait 卡住），Unix 只殺到 go run 包裝層，
// 真正的子行程繼續占著埠；而且只監看 app/ 與 config/
func TestRunDevRestartsOnChange(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a program")
	}
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	writeApp := func(marker string) {
		src := "package main\n\nimport (\n\t\"fmt\"\n\t\"net/http\"\n\t\"os\"\n)\n\n" +
			"func main() {\n" +
			"\thttp.HandleFunc(\"/\", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, \"" + marker + "\") })\n" +
			"\tif err := http.ListenAndServe(os.Getenv(\"DEVAPP_ADDR\"), nil); err != nil {\n" +
			"\t\tfmt.Fprintln(os.Stderr, err)\n\t\tos.Exit(1)\n\t}\n}\n"
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module devapp\n\ngo 1.24\n"), 0644)
	writeApp("v1")
	t.Setenv("DEVAPP_ADDR", addr)
	t.Chdir(dir)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runDev(ctx, ".", true, nil) }()

	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			if resp, err := http.Get("http://" + addr + "/"); err == nil {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if string(body) == want {
					return
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("app never served %q", want)
	}
	waitFor("v1")
	writeApp("v2")
	waitFor("v2") // 舊行程未釋放埠時，新行程 Listen 失敗，永遠等不到 v2

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runDev: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("runDev did not stop after cancel")
	}
	l2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("port still held after hyp run stopped: %v", err)
	}
	l2.Close()
}

// TestRunWatchesProjectFiles 迴歸測試（A1）：hyp run 監看專案的 .go / yaml（含 routers/、main.go），略過 .git、logs 等。
// 歷史 bug：只監看 app/ 與 config/，改 routers/ 或 main.go 不會重啟
func TestRunWatchesProjectFiles(t *testing.T) {
	for _, p := range []string{"main.go", filepath.Join("routers", "router.go"), filepath.Join("config", "config.yaml"), "go.mod"} {
		if !isWatchedFile(p) {
			t.Errorf("%s should trigger a rebuild", p)
		}
	}
	for _, p := range []string{"main_test.go", "hypgo.pid", filepath.Join("static", "app.js")} {
		if isWatchedFile(p) {
			t.Errorf("%s should not trigger a rebuild", p)
		}
	}
	for _, d := range []string{".git", ".hyp", "vendor", "logs", "tmp", "node_modules"} {
		if !skipWatchDir(d) {
			t.Errorf("directory %s should not be watched", d)
		}
	}
	for _, d := range []string{"routers", "app", "config"} {
		if skipWatchDir(d) {
			t.Errorf("directory %s should be watched", d)
		}
	}
}

// TestNewRefusesNonEmptyDir 迴歸測試（A2）：hyp new / hyp api 遇到非空的目標目錄時拒絕，不截斷既有檔案。
// 歷史 bug：不檢查目標目錄，對既有專案重跑會覆寫 go.mod、config.yaml 後才在半途失敗
func TestNewRefusesNonEmptyDir(t *testing.T) {
	offlineGo(t)
	for _, args := range [][]string{{"new", "proj"}, {"api", "proj"}} {
		t.Run(args[0], func(t *testing.T) {
			t.Chdir(t.TempDir())
			os.MkdirAll(filepath.Join("proj", "config"), 0755)
			os.WriteFile(filepath.Join("proj", "go.mod"), []byte("module keep\n"), 0644)
			os.WriteFile(filepath.Join("proj", "config", "config.yaml"), []byte("keep: true\n"), 0644)

			if err := runHyp(t, args...); err == nil {
				t.Error("expected an error for a non-empty target directory")
			}
			for path, want := range map[string]string{"go.mod": "module keep\n", filepath.Join("config", "config.yaml"): "keep: true\n"} {
				if got, _ := os.ReadFile(filepath.Join("proj", path)); string(got) != want {
					t.Errorf("%s was overwritten: %q", path, got)
				}
			}
		})
	}
}

// TestNewRejectsInvalidProjectName 迴歸測試（A3）：專案名稱必須是單一目錄名稱且為合法的 module 路徑。
// 歷史 bug：hyp new ../escaped 寫到 CWD 之外並產生 module ../escaped；"my app" 產生 module my app
func TestNewRejectsInvalidProjectName(t *testing.T) {
	offlineGo(t)
	root := t.TempDir()
	inner := filepath.Join(root, "inner")
	os.MkdirAll(inner, 0755)
	t.Chdir(inner)
	for _, args := range [][]string{{"new", "../escaped"}, {"api", "../escaped"}, {"new", "my app"}, {"api", "my app"}, {"new", "cli", "../escaped"}} {
		if err := runHyp(t, args...); err == nil {
			t.Errorf("hyp %v should fail", args)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "escaped")); err == nil {
		t.Error("project was written outside the working directory")
	}
	if _, err := os.Stat("my app"); err == nil {
		t.Error(`project "my app" was created`)
	}
}

// TestNewGoModUsesCLIVersion 迴歸測試（A4）：無法升級到 @latest 時，go.mod 使用 hyp 本身的版本。
// 歷史 bug：以 SSH git ls-remote 查 tag，失敗時退回 v0.8.5（沒有根 hypgo 套件，專案永遠編不過）
func TestNewGoModUsesCLIVersion(t *testing.T) {
	offlineGo(t)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "new", "webapp"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("webapp", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "github.com/maoxiaoyue/hypgo v" + Version; !strings.Contains(string(data), want) {
		t.Errorf("go.mod should require %s:\n%s", want, data)
	}
}

// TestMigrateDiffFailsWhenProjectCannotRun 迴歸測試（A5）：無法執行專案時 hyp migrate diff / snapshot 回錯。
// 歷史 bug：只讀 hyp 自己行程的 GlobalRegistry，印「No models registered」並 exit 0
func TestMigrateDiffFailsWhenProjectCannotRun(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, sub := range []string{"diff", "snapshot"} {
		if err := runHyp(t, "migrate", sub); err == nil {
			t.Errorf("hyp migrate %s should fail when the project cannot be run", sub)
		}
	}
}

// TestMigrateDiffRunsProject 迴歸測試（A5）：hyp migrate diff 執行使用者專案，以其註冊的 model 產生 CREATE TABLE。
// 歷史 bug：使用者的 model 只註冊在專案行程裡，hyp 永遠看不到
func TestMigrateDiffRunsProject(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	writeWidgetModel(t, "Name string `bun:\"name,notnull\"`", true)

	if err := runHyp(t, "migrate", "diff", "-o", "migs"); err != nil {
		t.Fatal(err)
	}
	ups, _ := filepath.Glob(filepath.Join("migs", "*_auto.up.sql"))
	if len(ups) != 1 {
		t.Fatalf("expected one up migration, got %v", ups)
	}
	up, _ := os.ReadFile(ups[0])
	// 與 bun CREATE TABLE 相同：字串為 VARCHAR、主鍵為表層級約束、不加 IF NOT EXISTS（先前為 IF NOT EXISTS 與 TEXT）
	if !strings.Contains(string(up), `CREATE TABLE "widgets" (`) || !strings.Contains(string(up), `"name" VARCHAR NOT NULL`) {
		t.Errorf("up migration missing CREATE TABLE widgets:\n%s", up)
	}
	if _, err := os.Stat(filepath.Join(".hyp", "schema_snapshot.json")); err != nil {
		t.Errorf("snapshot not written: %v", err)
	}
}

// runHypOutput 同 runHyp，另回傳命令輸出
func runHypOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	defer func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		resetFlags(rootCmd)
	}()
	rootCmd.SetArgs(args)
	err := rootCmd.Execute()
	return out.String(), err
}

// migrateProject 在暫存目錄建立以本機 hypgo 為依賴的專案並切換過去
func migrateProject(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module widgetapp\n\ngo 1.24\n\n"+
		"require github.com/maoxiaoyue/hypgo v0.0.0\n\n"+
		"replace github.com/maoxiaoyue/hypgo => "+filepath.ToSlash(root)+"\n"), 0644)
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	t.Chdir(dir)
}

// writeWidgetModel 寫入 main.go：Widget（id + fields）；register 為 false 時不註冊任何 model
func writeWidgetModel(t *testing.T, fields string, register bool) {
	t.Helper()
	reg := "func init() { migrate.GlobalRegistry().Register((*Widget)(nil)) }"
	if !register {
		reg = "var _ = migrate.GlobalRegistry"
	}
	src := `package main

import (
	"github.com/maoxiaoyue/hypgo"
	"github.com/maoxiaoyue/hypgo/pkg/migrate"
	"github.com/uptrace/bun"
)

type Widget struct {
	bun.BaseModel ` + "`bun:\"table:widgets\"`" + `

	ID int64 ` + "`bun:\"id,pk,autoincrement\"`" + `
	` + fields + `
}

` + reg + `

func main() {
	if err := hypgo.New().Run(); err != nil {
		panic(err)
	}
}
`
	if err := os.WriteFile("main.go", []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestMigrateDiffValidatesDialectAndSnapshot 迴歸測試（B）：--dialect 不分大小寫驗證；快照的方言 / 格式不符時失敗。
// 歷史 bug：--dialect 未驗證（pg 得到 PostgreSQL 引號搭配 MySQL 型別）；快照不記錄方言，換方言後每欄都被當成變更
func TestMigrateDiffValidatesDialectAndSnapshot(t *testing.T) {
	airulesProject(t) // 只有 go.mod 的專案：hyp migrate 以專案根目錄為準
	for _, sub := range []string{"diff", "snapshot"} {
		if err := runHyp(t, "migrate", sub, "--dialect", "oracle"); err == nil || !strings.Contains(err.Error(), "unsupported dialect") {
			t.Errorf("hyp migrate %s --dialect oracle: err = %v, want unsupported dialect", sub, err)
		}
	}

	os.MkdirAll(".hyp", 0755)
	snap := filepath.Join(".hyp", "schema_snapshot.json")
	os.WriteFile(snap, []byte(`{"version":2,"dialect":"postgres","tables":{"t":{"name":"t","columns":[]}}}`), 0644)
	if err := runHyp(t, "migrate", "diff", "-d", "MySQL"); err == nil || !strings.Contains(err.Error(), `taken with dialect "postgres"`) {
		t.Errorf("mysql diff against a postgres snapshot: err = %v", err)
	}
	os.WriteFile(snap, []byte(`{"tables":{"t":{"name":"t","columns":[]}}}`), 0644)
	if err := runHyp(t, "migrate", "diff"); err == nil || !strings.Contains(err.Error(), "older hyp migrate") {
		t.Errorf("legacy snapshot: err = %v", err)
	}
}

// TestMigrateDiffDestructiveGateAndRenames 迴歸測試（A10、A11、A12、B）：破壞性變更未加 --allow-destructive 時失敗且不寫檔、不更新快照；
// rename 提示產生 RENAME COLUMN、未加提示時印出提示；移除最後一個 model 產生 DROP TABLE（down 重建）；檔名為 golang-migrate 格式。
// 歷史 bug：DROP / 更名當成 DROP + ADD 且無任何警告；沒有 model 時直接返回，表永遠不會被刪；
// 檔名 20261026_143000_auto.up.sql 被解析為版本 20261026
func TestMigrateDiffDestructiveGateAndRenames(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	snapPath := filepath.Join(".hyp", "schema_snapshot.json")
	ups := func() []string {
		files, _ := filepath.Glob(filepath.Join("migs", "*.up.sql"))
		return files
	}
	lastUp := func() string {
		files := ups()
		data, _ := os.ReadFile(files[len(files)-1])
		return string(data)
	}

	writeWidgetModel(t, "Name string `bun:\"name,notnull\"`\n\tNote string", true)
	if err := runHyp(t, "migrate", "diff", "-o", "migs"); err != nil {
		t.Fatal(err)
	}
	if files := ups(); len(files) != 1 || !regexp.MustCompile(`^\d{14}_auto\.up\.sql$`).MatchString(filepath.Base(files[0])) {
		t.Fatalf("up files = %v, want <14-digit version>_auto.up.sql", files)
	}

	// 更名（有提示）+ 刪欄：未允許時失敗、不寫檔、快照不變
	writeWidgetModel(t, "Title string `bun:\"title,notnull\" migrate:\"renamed_from=name\"`", true)
	before, _ := os.ReadFile(snapPath)
	if err := runHyp(t, "migrate", "diff", "-o", "migs"); err == nil || !strings.Contains(err.Error(), "drops column widgets.note") {
		t.Fatalf("dropping a column without --allow-destructive: err = %v", err)
	}
	if after, _ := os.ReadFile(snapPath); len(ups()) != 1 || !bytes.Equal(before, after) {
		t.Fatal("a refused migration must not write files or update the snapshot")
	}
	if err := runHyp(t, "migrate", "diff", "-o", "migs", "--allow-destructive"); err != nil {
		t.Fatal(err)
	}
	if up := lastUp(); !strings.Contains(up, `ALTER TABLE "widgets" RENAME COLUMN "name" TO "title";`) ||
		!strings.Contains(up, `ALTER TABLE "widgets" DROP COLUMN "note";`) || strings.Contains(up, `ADD COLUMN "title"`) {
		t.Errorf("rename with hint + drop:\n%s", up)
	}

	// 未加提示的更名：印出提示
	writeWidgetModel(t, "Label string `bun:\"label\"`", true)
	out, err := runHypOutput(t, "migrate", "diff", "-o", "migs")
	if err == nil || !strings.Contains(out, `migrate:"renamed_from=title"`) {
		t.Errorf("rename without hint: err = %v, output:\n%s", err, out)
	}

	// 移除所有 model：DROP TABLE（受把關），down 重建
	writeWidgetModel(t, "Title string `bun:\"title,notnull\"`", false)
	if err := runHyp(t, "migrate", "diff", "-o", "migs"); err == nil || !strings.Contains(err.Error(), "drops table widgets") {
		t.Fatalf("removing the last model: err = %v", err)
	}
	if err := runHyp(t, "migrate", "diff", "-o", "migs", "--allow-destructive"); err != nil {
		t.Fatal(err)
	}
	files := ups()
	down, _ := os.ReadFile(strings.TrimSuffix(files[len(files)-1], ".up.sql") + ".down.sql")
	if len(files) != 3 || !strings.Contains(lastUp(), `DROP TABLE "widgets";`) || !strings.Contains(string(down), `CREATE TABLE "widgets" (`) {
		t.Errorf("drop table: files %v\nup:\n%s\ndown:\n%s", files, lastUp(), down)
	}
}

// healthConfig 在 CWD 寫入 config/config.yaml
func healthConfig(t *testing.T, addr string, tls bool) {
	t.Helper()
	os.MkdirAll("config", 0755)
	cfg := fmt.Sprintf("server:\n  addr: %s\n  tls:\n    enabled: %v\n", addr, tls)
	if err := os.WriteFile(filepath.Join("config", "config.yaml"), []byte(cfg), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestHealthHostPortAndPaths 迴歸測試（A6）：server.addr 帶主機時正確解析，未指定 --path 時 /health 404 會再試 /api/health。
// 歷史 bug：以 addr[1:] 取埠號（127.0.0.1:9999 → localhost:27.0.0.1:9999），路徑寫死 /api/health，並直接 os.Exit
func TestHealthHostPortAndPaths(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"success":true}`)) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	t.Chdir(t.TempDir())
	healthConfig(t, strings.TrimPrefix(srv.URL, "http://"), false)
	if err := runHyp(t, "health"); err != nil {
		t.Errorf("web project (/api/health): %v", err)
	}
	if err := runHyp(t, "health", "--path", "/missing"); err == nil {
		t.Error("an explicit --path returning 404 should fail")
	}
}

// TestHealthUsesTLS 迴歸測試（A6）：server.tls.enabled 時以 https 檢查（loopback 允許自簽憑證）。
// 歷史 bug：一律用 http，TLS 專案永遠檢查失敗
func TestHealthUsesTLS(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"status":"ok"}`)) })
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	t.Chdir(t.TempDir())
	healthConfig(t, strings.TrimPrefix(srv.URL, "https://"), true)
	if err := runHyp(t, "health"); err != nil {
		t.Errorf("TLS health check: %v", err)
	}
}

// TestGenerateEmptyNameNoPanic 迴歸測試（A7）：hyp generate 的空名稱回錯而非 panic。
// 歷史 bug：先取 name[:1] 才驗證，空字串直接 panic
func TestGenerateEmptyNameNoPanic(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, kind := range []string{"controller", "model", "service", "command", "view", "proto"} {
		err := runHyp(t, "generate", kind, "")
		if err == nil || strings.HasPrefix(err.Error(), "panic") {
			t.Errorf("hyp generate %s \"\": want a validation error, got %v", kind, err)
		}
	}
}

// TestAPIDockerfileMatchesGoDirective 迴歸測試（A8）：hyp api 的 Dockerfile 基底映像與 go.mod 的 go 版本一致。
// 歷史 bug：FROM golang:1.21-alpine 但 go.mod 為 go 1.24（官方映像 GOTOOLCHAIN=local，go mod download 失敗）
func TestAPIDockerfileMatchesGoDirective(t *testing.T) {
	offlineGo(t)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "api", "shop"); err != nil {
		t.Fatal(err)
	}
	gomod, _ := os.ReadFile(filepath.Join("shop", "go.mod"))
	m := regexp.MustCompile(`(?m)^go (\d+\.\d+)`).FindStringSubmatch(string(gomod))
	if m == nil {
		t.Fatalf("no go directive in go.mod:\n%s", gomod)
	}
	dockerfile, _ := os.ReadFile(filepath.Join("shop", "Dockerfile"))
	if want := "FROM golang:" + m[1] + "-alpine"; !strings.Contains(string(dockerfile), want) {
		t.Errorf("Dockerfile should use %q", want)
	}
}

// TestLintFailsWithoutLintSection 迴歸測試（B1）：manifest 沒有 lint 區段時 hyp lint 失敗。
// 歷史 bug：印「Nothing to check」並 exit 0，CI gate 靜默通過
func TestLintFailsWithoutLintSection(t *testing.T) {
	t.Chdir(t.TempDir())
	os.MkdirAll(".hyp", 0755)
	os.WriteFile(filepath.Join(".hyp", "context.yaml"), []byte("routes: []\n"), 0644)
	if err := runHyp(t, "lint", "--no-refresh"); err == nil {
		t.Error("hyp lint should fail when the manifest has no lint section")
	}
}

// TestLintRejectsPackagesWithoutDeep 迴歸測試（B1）：未帶 --deep 時給套件參數回錯。
// 歷史 bug：套件參數被靜默忽略
func TestLintRejectsPackagesWithoutDeep(t *testing.T) {
	t.Chdir(t.TempDir())
	os.MkdirAll(".hyp", 0755)
	os.WriteFile(filepath.Join(".hyp", "context.yaml"), []byte("lint:\n  total: 0\n  with_schema: 0\n  coverage: 0/0\n"), 0644)
	if err := runHyp(t, "lint", "--no-refresh", "./pkg/..."); err == nil {
		t.Error("hyp lint ./pkg/... without --deep should fail")
	}
}

// TestNewWebRoutesUseSchema 迴歸測試（B2）：hyp new 的路由全部以 r.Schema(...).Handle 註冊。
// 歷史 bug：首頁以 r.GET("/", home.Home) 註冊、沒有 Schema，全新專案的 hyp lint 即失敗
func TestNewWebRoutesUseSchema(t *testing.T) {
	offlineGo(t)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "new", "webapp"); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join("webapp", "routers", "router.go"))
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`\br\.(GET|POST|PUT|PATCH|DELETE|Any|Handle)\(`).Find(src); m != nil {
		t.Errorf("route registered without Schema: %s", m)
	}
	if !strings.Contains(string(src), "Path:       \"/\",") {
		t.Errorf("home route should be declared with r.Schema:\n%s", src)
	}
}

// TestAIRulesDiffLogReadsDir 迴歸測試（B3）：ai-rules 讀 --dir 底下的 .hyp/config.json 決定是否寫入 diff-log 指令。
// 歷史 bug：一律讀 CWD 的 .hyp/config.json
func TestAIRulesDiffLogReadsDir(t *testing.T) {
	proj := t.TempDir()
	os.MkdirAll(filepath.Join(proj, ".hyp"), 0755)
	os.WriteFile(filepath.Join(proj, ".hyp", "config.json"), []byte(`{"diff_log": true}`), 0644)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "ai-rules", "--dir", proj, "--only", "claude"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(proj, "CLAUDE.md"))
	if !strings.Contains(string(data), "hyp diff-log") {
		t.Error("diff_log enabled in --dir project, but CLAUDE.md has no diff-log instruction")
	}
}

// TestAIRulesWriteErrorFails 迴歸測試（B4）：ai-rules 寫檔失敗時回錯。
// 歷史 bug：錯誤只印到 stderr，仍 exit 0
func TestAIRulesWriteErrorFails(t *testing.T) {
	proj := t.TempDir()
	os.MkdirAll(filepath.Join(proj, "CLAUDE.md"), 0755) // 目標路徑是目錄 → 寫檔必定失敗
	if err := runHyp(t, "ai-rules", "--dir", proj, "--only", "claude"); err == nil {
		t.Error("hyp ai-rules should fail when a file cannot be written")
	}
}

// TestContextRejectsUnknownFormat 迴歸測試（B7）：hyp context -f 只接受 yaml / json。
// 歷史 bug：未知格式靜默改輸出 YAML
func TestContextRejectsUnknownFormat(t *testing.T) {
	t.Chdir(t.TempDir())
	err := runHyp(t, "context", "-f", "xml")
	if err == nil || !strings.Contains(err.Error(), "format") {
		t.Errorf("want an unknown-format error, got %v", err)
	}
}

// TestTestgenFileShorthand 迴歸測試（B8）：hyp testgen 提供 wiki 記載的 -f 縮寫。
// 歷史 bug：wiki 記載 -f, --file，實際只有 --file
func TestTestgenFileShorthand(t *testing.T) {
	if f := testgenCmd.Flags().ShorthandLookup("f"); f == nil || f.Name != "file" {
		t.Errorf("-f should be the shorthand of --file, got %v", f)
	}
}

// TestNewHomePageUsesEmbeddedTemplate 迴歸測試（scaffold 首頁 404）：首頁以 embed 打包的樣板渲染。
// 歷史 bug：以相對路徑 c.File("templates/welcome.html") 送出，工作目錄不是專案根目錄時
// （從 routers/ 執行的 contract 測試、從別處啟動的伺服器）一律 404，{{.Title}} 也從未渲染
func TestNewHomePageUsesEmbeddedTemplate(t *testing.T) {
	offlineGo(t)
	t.Chdir(t.TempDir())
	if err := runHyp(t, "new", "webapp"); err != nil {
		t.Fatal(err)
	}
	home, _ := os.ReadFile(filepath.Join("webapp", "app", "controllers", "home.go"))
	if strings.Contains(string(home), "c.File(") || !strings.Contains(string(home), `c.HTML(200, "welcome.html"`) {
		t.Errorf("home controller should render the embedded template:\n%s", home)
	}
	tmpl, err := os.ReadFile(filepath.Join("webapp", "templates", "templates.go"))
	if err != nil || !strings.Contains(string(tmpl), "//go:embed *.html") {
		t.Errorf("templates/templates.go missing or not embedding: %v", err)
	}
	router, _ := os.ReadFile(filepath.Join("webapp", "routers", "router.go"))
	if !strings.Contains(string(router), "r.SetHTMLTemplate(templates.HTML)") {
		t.Error("router.go should install the embedded template set")
	}
}

// TestMigrateDiffRiskyGate 迴歸測試：會在既有資料上失敗的變更（SET NOT NULL、ADD UNIQUE）未加 --allow-risky 時
// 失敗且不寫檔、不更新快照；MySQL 另外提醒 DDL 不能回滾。
// 歷史 bug：這兩種變更不需要任何旗標
func TestMigrateDiffRiskyGate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a project against the local hypgo module")
	}
	migrateProject(t)
	snapPath := filepath.Join(".hyp", "schema_snapshot.json")
	ups := func() []string {
		files, _ := filepath.Glob(filepath.Join("migs", "*.up.sql"))
		return files
	}

	writeWidgetModel(t, "Code string `bun:\"code\"`", true)
	if err := runHyp(t, "migrate", "diff", "-o", "migs", "-d", "mysql"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(snapPath)

	writeWidgetModel(t, "Code string `bun:\"code,notnull,unique\"`", true)
	err := runHyp(t, "migrate", "diff", "-o", "migs", "-d", "mysql")
	if err == nil {
		t.Fatal("SET NOT NULL / ADD UNIQUE went through without --allow-risky")
	}
	for _, want := range []string{"sets widgets.code NOT NULL", "UNIQUE constraint on widgets (code)", "--allow-risky", "cannot roll back DDL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
	if after, _ := os.ReadFile(snapPath); len(ups()) != 1 || !bytes.Equal(before, after) {
		t.Fatal("a refused migration must not write files or update the snapshot")
	}
	// --allow-destructive 不放行這一類
	if err := runHyp(t, "migrate", "diff", "-o", "migs", "-d", "mysql", "--allow-destructive"); err == nil {
		t.Error("--allow-destructive should not allow risky changes")
	}
	if err := runHyp(t, "migrate", "diff", "-o", "migs", "-d", "mysql", "--allow-risky"); err != nil {
		t.Fatal(err)
	}
	if len(ups()) != 2 {
		t.Errorf("up files = %v, want 2", ups())
	}
}
