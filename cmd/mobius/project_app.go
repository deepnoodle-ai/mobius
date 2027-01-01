package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/deepnoodle-ai/wonton/cli"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	"golang.org/x/net/html"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

func registerProjectAppPushCommand(app *cli.App) {
	app.Group("projects").Command("push-app").
		Description("Push an app draft for review. Sign in with mobius auth login as a project manager.").
		AddArg(&cli.Arg{Name: "project-id", Description: "The project's ID.", Required: true}).
		AddArg(&cli.Arg{
			Name: "dir", Required: true,
			Description: "App directory with app.json and dist/index.html. Skips dotfiles, hidden directories, node_modules and top-level dist. A non-UTF-8 source or one over 512 KiB stops the push.",
		}).
		Flags(
			cli.Bool("build", "").Help("Run npm ci, check and build locally in a temporary copy of the sources. Only use with trusted code."),
			cli.Bool("dry-run", "").Help("Print the bundle without uploading it."),
		).
		Use(requireAuth()).
		Run(func(ctx *cli.Context) error {
			body, err := projectAppBundle(ctx.Context(), ctx.Arg(1), ctx.Bool("build"), ctx.Stderr())
			if err != nil {
				return err
			}
			// Check the actual wire size. Escaping JSON can expand a valid
			// set of source files beyond the server's request limit.
			data, err := json.Marshal(body)
			if err != nil {
				return err
			}
			if len(data) > 10_000_000 {
				return fmt.Errorf("encoded app is %d bytes. Reduce the bundle to 10,000,000 bytes or less", len(data))
			}
			if ctx.Bool("dry-run") {
				return printDryRun(ctx, body)
			}
			mc, err := clientFromContext(ctx)
			if err != nil {
				return err
			}
			resp, err := mc.RawClient().CreateProjectAppVersionWithBodyWithResponse(
				ctx.Context(), ctx.Arg(0), "application/json", bytes.NewReader(data),
			)
			if err != nil {
				return err
			}
			return printResponse(ctx, "createProjectAppVersion", resp.StatusCode(), resp.Body)
		})
}

func projectAppBundle(ctx context.Context, dir string, build bool, log io.Writer) (*api.CreateProjectAppVersionRequest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var body api.CreateProjectAppVersionRequest
	total := 0
	manifest := false
	err = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || path == "dist" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s must be a regular file, not a link or special file", path)
		}
		if len(body.Files) >= 300 {
			return fmt.Errorf("an app may have at most 300 source files")
		}
		text, err := appText(root, path, 512<<10)
		if err != nil {
			return err
		}
		total += len(text)
		if total > 4<<20 {
			return fmt.Errorf("app sources exceed 4 MiB")
		}
		body.Files = append(body.Files, api.ProjectAppSourceFile{Path: path, Content: text})
		if path == "app.json" {
			manifest = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !manifest {
		return nil, fmt.Errorf("missing app.json in %s", dir)
	}
	if build {
		body.Screen, err = buildProjectApp(ctx, body.Files, log)
	} else {
		body.Screen, err = appScreen(root)
	}
	if err != nil {
		return nil, err
	}
	return &body, nil
}

func appScreen(root *os.Root) (string, error) {
	info, err := root.Lstat("dist")
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("expected a dist directory with dist/index.html. Build the app first or use --build")
	}
	screen, err := appText(root, "dist/index.html", 2<<20)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(screen) == "" {
		return "", fmt.Errorf("dist/index.html is empty")
	}
	if err := checkAppScreen(screen); err != nil {
		return "", err
	}
	return screen, nil
}

// The preview runs only inline scripts and styles. Parse tags rather
// than matching strings inside a bundled script or comment.
func checkAppScreen(screen string) error {
	z := html.NewTokenizer(strings.NewReader(screen))
	var inStyle bool
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				return nil
			}
			return z.Err()
		case html.EndTagToken:
			inStyle = false
		case html.TextToken:
			if inStyle && importsStylesheet(z.Text()) {
				return fmt.Errorf("dist/index.html imports a stylesheet. Inline the CSS instead of using @import")
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			inStyle = tag.Data == "style"
			if tag.Data != "script" && tag.Data != "link" {
				continue
			}
			var src, href, stylesheet bool
			for _, attr := range tag.Attr {
				switch attr.Key {
				case "src":
					src = true
				case "href":
					href = true
				case "rel":
					for _, rel := range strings.Fields(attr.Val) {
						if strings.EqualFold(rel, "stylesheet") {
							stylesheet = true
						}
					}
				}
			}
			if (tag.Data == "script" && src) || (tag.Data == "link" && href && stylesheet) {
				return fmt.Errorf("dist/index.html links a script or stylesheet. Build a single HTML file with scripts and styles inlined")
			}
		}
	}
}

// A CSS comment or a quoted string can mention @import without loading a file.
func importsStylesheet(text []byte) bool {
	input := parse.NewInputBytes(text)
	defer input.Restore()
	lexer := css.NewLexer(input)
	for {
		kind, token := lexer.Next()
		if kind == css.ErrorToken {
			return false
		}
		if kind == css.AtKeywordToken && bytes.EqualFold(token, []byte("@import")) {
			return true
		}
	}
}

func appText(root *os.Root, path string, limit int64) (string, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", path)
	}
	f, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > limit {
		return "", fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	text := string(data)
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", fmt.Errorf("%s must be UTF-8 text", path)
	}
	return text, nil
}

// Build only the files being uploaded. The working tree, its installed
// dependencies and any stale dist output stay out of the build.
func buildProjectApp(ctx context.Context, files []api.ProjectAppSourceFile, log io.Writer) (string, error) {
	dir, err := os.MkdirTemp("", "mobius-app-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	for _, file := range files {
		path := filepath.Join(dir, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(file.Content), 0600); err != nil {
			return "", err
		}
	}
	for _, args := range [][]string{
		{"ci", "--ignore-scripts", "--prefer-offline", "--no-audit", "--no-fund", "--loglevel=error"},
		{"run", "--silent", "check"},
		{"run", "--silent", "build"},
	} {
		cmd := exec.CommandContext(ctx, "npm", args...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("npm %s: %w", strings.Join(args, " "), err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return appScreen(root)
}
