package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/wonton/cli"
)

// `library get-file-content` writes the file. The bytes come from file
// storage unchanged, and the Mobius credential does not go there.
func TestLibraryGetFileContent(t *testing.T) {
	const file = `{"b": 1,   "a": [2]}` + "\n"
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("file storage got Authorization %q", got)
		}
		if r.URL.Path == "/drop" {
			panic(http.ErrAbortHandler)
		}
		if r.URL.Path != "/ok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(file))
	}))
	defer storage.Close()
	link := "/ok"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path != "/v1/library/files/file_1/content":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such file"}}`))
		case r.URL.Query().Get("inline") == "true":
			_, _ = w.Write([]byte(file))
		default:
			_, _ = w.Write([]byte(`{"artifact_id":"art_1","url":"` + storage.URL + link + `","expires_at":"2026-12-31T00:00:00Z"}`))
		}
	}))
	defer api.Close()
	run := func(args ...string) *cli.TestResult {
		t.Helper()
		args = append([]string{"library", "get-file-content"}, args...)
		return newApp().Test(t, cli.TestArgs(append(args, "--api-url", api.URL, "--api-key", "mbx_test")...))
	}

	for _, args := range [][]string{{"file_1"}, {"file_1", "--inline"}, {"file_1", "--output", "yaml"}} {
		if got := run(args...); !got.Success() || got.Stdout != file {
			t.Fatalf("%v wrote %q, %v", args, got.Stdout, got.Err)
		}
	}
	if got := run("file_1", "--url", "--output", "pretty"); !strings.Contains(got.Stdout, storage.URL+"/ok") {
		t.Fatalf("--url printed no whole link:\n%s", got.Stdout)
	}
	if got := run("file_1", "--url", "--inline"); got.Success() {
		t.Fatal("--url with --inline succeeded")
	}
	if got := run("file_2"); got.Success() || got.Stdout != "" {
		t.Fatalf("a missing file wrote %q", got.Stdout)
	}
	link = "/drop?X-Signature=secret"
	if got := run("file_1"); got.Success() || strings.Contains(got.Err.Error()+got.Stderr, "secret") {
		t.Fatalf("a dropped download succeeded or printed its link: %v\n%s", got.Err, got.Stderr)
	}
	link = "/expired"
	if got := run("file_1"); got.Success() || got.Stdout != "" {
		t.Fatalf("a refused download wrote %q", got.Stdout)
	}
}

// A file someone else wrote cannot drive the reader's terminal, wherever in
// the file the escape is.
func TestWriteToTerminalShowsControlCharacters(t *testing.T) {
	pad := strings.Repeat("é", 5000)
	var out strings.Builder
	if err := writeToTerminal(&out, strings.NewReader(pad+"\x1b]52;c;x\a\u009b2J\x7f\tok\r\nsafe\rrm\u202e\u2066\r")); err != nil {
		t.Fatal(err)
	}
	if want := pad + "^[]52;c;x^G<U+009B>2J^?\tok\r\nsafe^Mrm<U+202E><U+2066>^M"; out.String() != want {
		t.Fatalf("wrote %q", strings.TrimPrefix(out.String(), pad))
	}
}

func TestIsBinary(t *testing.T) {
	for content, want := range map[string]bool{
		"": false, "# Notes": false, `{"a":1}`: false, "<svg/>": false,
		"%PDF-1.7": true, "PK\x03\x04": true, "\x00\x01": true,
	} {
		if got := isBinary([]byte(content)); got != want {
			t.Errorf("isBinary(%q) = %v", content, got)
		}
	}
}
