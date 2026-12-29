package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

// registerSkillMoveCommand adds `skills move`. The API moves a skill through
// updateSkill, which takes project_id on its own; this command keeps the move
// a separate act with its one flag, and accepts "" to leave a project.
func registerSkillMoveCommand(app *cli.App) {
	app.Group("skills").Command("move").
		Description("Move a skill into a project, or out of one with --project-id \"\"").
		AddArg(&cli.Arg{Name: "skill-id", Description: "Skill ID.", Required: true}).
		Flags(
			cli.String("project-id", "").Help("[required] Target project ID to move the skill into, or empty string to move the skill out of its project so it becomes private to the caller."),
			cli.String("file", "f").Help("Request body from a file (JSON or YAML, '-' for stdin). Flags override file contents."),
			cli.Bool("dry-run", "").Help("Print the assembled request body and exit without sending it."),
		).
		Use(requireAuth()).
		Run(func(ctx *cli.Context) error {
			mc, err := clientFromContext(ctx)
			if err != nil {
				return err
			}
			// Only project_id is legal here, so any other key in --file is an
			// error instead of an edit.
			var move struct {
				ProjectID *string `json:"project_id"`
			}
			if err := readJSONBody(ctx, &move); err != nil {
				return err
			}
			if ctx.IsSet("project-id") {
				v := ctx.String("project-id")
				move.ProjectID = &v
			}
			if move.ProjectID == nil {
				return fmt.Errorf("--project-id is required (or supply it via --file)")
			}
			body := api.UpdateSkillRequest{ProjectId: move.ProjectID}
			if ctx.Bool("dry-run") {
				return printDryRun(ctx, body)
			}
			resp, err := mc.RawClient().UpdateSkillWithResponse(ctx.Context(), ctx.Arg(0), body)
			if err != nil {
				return err
			}
			return printResponse(ctx, "updateSkill", resp.StatusCode(), resp.Body)
		})
}

// registerSkillImportCommands adds the skill import command. It is
// hand-written (the generator skips importSkill) so it takes the skill
// document itself as its argument — a Claude Code or Dive-style markdown
// file, sent verbatim — instead of a JSON request body wrapping it. Given a
// skill folder, or a SKILL.md inside one, it also sends the folder's
// supporting files.
func registerSkillImportCommands(app *cli.App) {
	importFlags := []cli.Flag{
		cli.String("name", "").Help("Override the skill name derived from the document."),
		cli.Bool("dry-run", "").Help("Print the assembled request body and exit without sending it."),
	}
	docArg := &cli.Arg{Name: "path", Description: "Skill folder, skill document path (markdown, optionally with YAML frontmatter), or '-' for stdin.", Required: true}

	app.Group("skills").Command("import").
		Description("Import skill").
		AddArg(docArg).
		Flags(importFlags...).
		Use(requireAuth()).
		Run(func(ctx *cli.Context) error {
			body, err := skillImportBody(ctx)
			if err != nil {
				return err
			}
			if ctx.Bool("dry-run") {
				return printDryRun(ctx, body)
			}
			mc, err := clientFromContext(ctx)
			if err != nil {
				return err
			}
			resp, err := mc.RawClient().ImportSkillWithResponse(ctx.Context(), *body)
			if err != nil {
				return err
			}
			return printResponse(ctx, "importSkill", resp.StatusCode(), resp.Body)
		})
}

// skillImportBody reads the skill document named by the path argument ('-'
// for stdin) verbatim — no --var substitution, no JSON/YAML parsing — and
// wraps it in the import request. A folder, or a file named SKILL.md, is a
// skill folder: its supporting files ride along in the request.
func skillImportBody(ctx *cli.Context) (*api.ImportSkillRequest, error) {
	path := ctx.Arg(0)
	folder := ""
	if path != "-" {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			folder = path
			path = filepath.Join(path, "SKILL.md")
		} else if filepath.Base(path) == "SKILL.md" {
			folder = filepath.Dir(path)
		}
	}
	data, _, err := readBodyBytes(ctx, path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("skill document %s is empty", path)
	}
	body := &api.ImportSkillRequest{Content: string(data)}
	if ctx.IsSet("name") {
		name := ctx.String("name")
		body.Name = &name
	}
	if folder != "" {
		files, err := skillFolderFiles(ctx, folder)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			body.Files = &files
		}
	}
	return body, nil
}

// maxSkillFileBytes is the server's per-file limit for supporting files.
const maxSkillFileBytes = 512 * 1024

// skillPathRE matches the supporting-file paths the server accepts: a root
// LICENSE file, or a file under one of the bundle folders.
var skillPathRE = regexp.MustCompile(`^(LICENSE(\.txt|\.md)?|(references|scripts|assets|examples|tests)/.+)$`)

// skillFolderFiles collects a skill folder's supporting text files, keyed by
// slash-separated path relative to the folder. Hidden entries (.git,
// .DS_Store) are ignored. Other files the server would refuse — outside the
// bundle folders, or not UTF-8 text — are skipped with a warning; the server
// enforces the count and size limits.
func skillFolderFiles(ctx *cli.Context, folder string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == folder {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "SKILL.md" {
			return nil
		}
		if !d.Type().IsRegular() || !skillPathRE.MatchString(rel) {
			ctx.Warn("skipped %s: supporting files go under references/, assets/, examples/, tests/ or scripts/", rel)
			return nil
		}
		if info, err := d.Info(); err == nil && info.Size() > maxSkillFileBytes {
			ctx.Warn("skipped %s: supporting files can be up to 512 KiB", rel)
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
			ctx.Warn("skipped %s: only UTF-8 text files can be imported", rel)
			return nil
		}
		files[rel] = string(data)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}
