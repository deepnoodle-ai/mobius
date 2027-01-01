package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/mobius/mobius/api"
	"github.com/deepnoodle-ai/wonton/assert"
	"github.com/deepnoodle-ai/wonton/cli"
)

func localApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for path, text := range map[string]string{
		"app.json":                      `{"name":"Deals"}`,
		"src/main.ts":                   "const name = '${NAME}'",
		"dist/index.html":               "<main>Deals</main>",
		"dist/server.js":                "omit",
		"src/node_modules/pkg/index.js": "omit",
		".git/config":                   "omit",
		".env.local":                    "omit",
	} {
		file := filepath.Join(dir, path)
		assert.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		assert.NoError(t, os.WriteFile(file, []byte(text), 0600))
	}
	return dir
}

func TestProjectsPushApp(t *testing.T) {
	resetActiveAuth(t)
	var got api.CreateProjectAppVersionRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v1/projects/prj_1/app/versions", r.URL.Path)
		assert.Equal(t, "Bearer mbc_test", r.Header.Get("Authorization"))
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"av_1","version":1,"live":false}`)
	}))
	defer srv.Close()
	result := newApp().Test(t, cli.TestArgs("projects", "push-app", "prj_1", localApp(t), "--api-url", srv.URL, "--api-key", "mbc_test"))
	assert.True(t, result.Success(), "%v %s", result.Err, result.Stderr)
	assert.Contains(t, result.Stdout, "av_1")
	assert.Equal(t, "<main>Deals</main>", got.Screen)
	assert.Equal(t, []api.ProjectAppSourceFile{
		{Path: "app.json", Content: `{"name":"Deals"}`},
		{Path: "src/main.ts", Content: "const name = '${NAME}'"},
	}, got.Files)
}

func TestProjectsPushAppRejectsBadFiles(t *testing.T) {
	for _, path := range []string{"app.json", "dist/index.html", "src/link", "src/binary", "src/large", "dist"} {
		t.Run(path, func(t *testing.T) {
			dir := localApp(t)
			file := filepath.Join(dir, path)
			switch path {
			case "src/link":
				assert.NoError(t, os.Symlink(filepath.Join(dir, "app.json"), file))
			case "dist":
				assert.NoError(t, os.Rename(file, file+"2"))
				assert.NoError(t, os.Symlink(file+"2", file))
			case "src/binary":
				assert.NoError(t, os.WriteFile(file, []byte{0xff}, 0600))
			case "src/large":
				assert.NoError(t, os.WriteFile(file, []byte(strings.Repeat("x", 512<<10+1)), 0600))
			default:
				assert.NoError(t, os.Remove(file))
			}
			_, err := projectAppBundle(t.Context(), dir, false, io.Discard)
			if err == nil {
				t.Fatalf("accepted bad %s", path)
			}
		})
	}
}

func TestProjectsPushAppBuild(t *testing.T) {
	if _, err := exec.LookPath("npm"); err != nil {
		t.Skip("npm unavailable")
	}
	dir := localApp(t)
	write := func(path, text string) {
		assert.NoError(t, os.WriteFile(filepath.Join(dir, path), []byte(text), 0600))
	}
	write("package-lock.json", `{"name":"app","version":"1.0.0","lockfileVersion":3,"packages":{"":{}}}`)
	write("package.json", `{"name":"app","version":"1.0.0","scripts":{"check":"node check.js","build":"node build.js"}}`)
	write("check.js", `const fs=require("fs"); if(fs.existsSync("dist")||fs.existsSync(".env.local"))process.exit(1);fs.mkdirSync("dist")`)
	write("build.js", `require("fs").copyFileSync("src/main.ts","dist/index.html")`)
	result := newApp().Test(t, cli.TestArgs("projects", "push-app", "prj_1", dir, "--api-key", "mbc_test", "--build", "--dry-run"))
	assert.True(t, result.Success(), "%v %s", result.Err, result.Stderr)
	var body api.CreateProjectAppVersionRequest
	assert.NoError(t, json.Unmarshal([]byte(result.Stdout), &body))
	assert.Equal(t, "const name = '${NAME}'", body.Screen)
	original, err := os.ReadFile(filepath.Join(dir, "dist/index.html"))
	assert.NoError(t, err)
	assert.Equal(t, "<main>Deals</main>", string(original))
	write("check.js", "process.exit(1)")
	_, err = projectAppBundle(t.Context(), dir, true, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("failed check: %v", err)
	}
}

func TestProjectsPushAppChecksEncodedSizeBeforeUpload(t *testing.T) {
	dir := localApp(t)
	// Each control character needs six bytes in the encoded request.
	large := strings.Repeat("\x01", 2<<20)
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "dist/index.html"), []byte(large), 0600))
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("oversized push reached the server")
	}))
	defer srv.Close()
	result := newApp().Test(t, cli.TestArgs("projects", "push-app", "prj_1", dir, "--api-url", srv.URL, "--api-key", "mbc_test"))
	if result.Err == nil || !strings.Contains(result.Err.Error(), "10,000,000") {
		t.Fatalf("expected encoded size error, got %v", result.Err)
	}
}

func TestProjectsPushAppNeedsInlineCode(t *testing.T) {
	dir := localApp(t)
	for _, screen := range []string{
		`<script type="module" src="/assets/main.js"></script>`,
		`<link href='style.css' rel="alternate StyleSheet">`,
		`<SCRIPT SRC="https://example.com/app.js"></SCRIPT>`,
	} {
		assert.NoError(t, os.WriteFile(filepath.Join(dir, "dist/index.html"), []byte(screen), 0600))
		_, err := projectAppBundle(t.Context(), dir, false, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "inlined") {
			t.Fatalf("linked asset %s: %v", screen, err)
		}
	}
	assert.NoError(t, checkAppScreen(`<link rel="icon" href="data:,"><style>p{}</style><!-- <script src="test.js"> --><script>const code='<script src="test.js">'</script>`))
}

func TestProjectsPushAppInlineStyles(t *testing.T) {
	err := checkAppScreen(`<style>/* theme */ @IMPORT url('theme.css');</style>`)
	if err == nil || !strings.Contains(err.Error(), "@import") {
		t.Fatalf("expected linked CSS error, got %v", err)
	}
	assert.NoError(t, checkAppScreen(`<style>/* @import */ p::before{content:"@import"}</style>`))
}

func TestProjectsPushAppLockfileUsesSourceLimit(t *testing.T) {
	dir := localApp(t)
	file := filepath.Join(dir, "package-lock.json")
	assert.NoError(t, os.WriteFile(file, []byte(strings.Repeat(" ", 512<<10+1)), 0600))
	for _, build := range []bool{false, true} {
		_, err := projectAppBundle(t.Context(), dir, build, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "package-lock.json exceeds 524288 bytes") {
			t.Fatalf("build=%v: expected server file limit, got %v", build, err)
		}
	}
}
