package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/deepnoodle-ai/wonton/cli"

	"github.com/deepnoodle-ai/mobius/mobius/api"
)

// registerLibraryContentCommand adds `library get-file-content`. It is
// hand-written because the operation answers with a download link by default,
// and a command with this name should write the file itself.
func registerLibraryContentCommand(app *cli.App) {
	app.Group("library").Command("get-file-content").
		Description("Write a library file's content to stdout").
		AddArg(&cli.Arg{Name: "file-id", Description: "Library file ID (`file_...`), which is not an artifact ID.", Required: true}).
		Flags(
			cli.String("artifact-id", "").Help("A version of this file's lineage. Omit for the current one."),
			cli.Bool("url", "").Help("Print a short-lived download link and the file's type and size instead of the content."),
			cli.Bool("inline", "").Help("Read the content through the Mobius API (10 MB at most) instead of from file storage."),
		).
		Use(requireAuth()).
		Run(runLibraryFileContent)
}

func runLibraryFileContent(ctx *cli.Context) error {
	if ctx.Bool("url") && ctx.Bool("inline") {
		return fmt.Errorf("--url and --inline cannot be used together")
	}
	mc, err := clientFromContext(ctx)
	if err != nil {
		return err
	}
	client := mc.RawClient()
	fileID := api.LibraryFileIdParam(ctx.Arg(0))
	params := &api.GetLibraryFileContentParams{}
	if v := ctx.String("artifact-id"); v != "" {
		params.ArtifactId = &v
	}
	if ctx.Bool("inline") {
		inline := true
		params.Inline = &inline
	}
	resp, err := client.GetLibraryFileContentWithResponse(ctx.Context(), fileID, params)
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusOK || ctx.Bool("url") {
		return printResponse(ctx, "getLibraryFileContent", resp.StatusCode(), resp.Body)
	}
	if ctx.Bool("inline") {
		return writeFileContent(ctx, strings.NewReader(string(resp.Body)))
	}
	if resp.JSON200 == nil || resp.JSON200.Url == "" {
		return fmt.Errorf("the server returned no download link")
	}
	return downloadFileContent(ctx, resp.JSON200.Url)
}

// downloadFileContent streams a signed link to stdout. The link carries its
// own permission, so the request sends no Mobius credential.
func downloadFileContent(ctx *cli.Context, link string) error {
	req, err := http.NewRequestWithContext(ctx.Context(), http.MethodGet, link, nil)
	if err != nil {
		return fmt.Errorf("download file: the link is not valid")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// A large file may take minutes, so only the wait for the reply is limited.
	transport.ResponseHeaderTimeout = 60 * time.Second
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return fmt.Errorf("download file: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return &cli.ExitError{
			Code:    exitCodeForStatus(resp.StatusCode),
			Message: fmt.Sprintf("download file: file storage answered HTTP %d", resp.StatusCode),
		}
	}
	return writeFileContent(ctx, resp.Body)
}

// writeFileContent copies the bytes to stdout unchanged. It refuses to write
// a binary file to a terminal, which would garble it.
func writeFileContent(ctx *cli.Context, content io.Reader) error {
	if ctx.Bool("quiet") {
		return nil
	}
	if stdoutIsTerminal(ctx) {
		buffered := bufio.NewReader(content)
		head, err := buffered.Peek(512)
		if err != nil && err != io.EOF {
			return fmt.Errorf("download file: %w", err)
		}
		if isBinary(head) {
			return fmt.Errorf("this is a binary file. Send it to a file (`> name`), or pass --url for a download link")
		}
		content = buffered
	}
	if _, err := io.Copy(ctx.Stdout(), content); err != nil {
		return fmt.Errorf("download file: %w", err)
	}
	return nil
}

func isBinary(head []byte) bool {
	return !strings.HasPrefix(http.DetectContentType(head), "text/")
}
