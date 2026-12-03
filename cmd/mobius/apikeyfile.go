package main

// MOBIUS_API_KEY_FILE names a file that holds the API key. It exists for
// credentials that another process renews while the CLI runs: Mobius
// Developer gives each coding agent a short-lived token in a file and replaces
// the file about every 45 minutes. So the CLI never keeps the key it read.
// Each command reads the file when it starts, and the client reads it again
// before each request, so a long-running command such as `mobius worker`
// also sends the renewed token.
//
// The writer replaces the file by writing a temporary file in the same
// directory and renaming it over the old one. A plain read then sees either
// the old token or the new one, never half of one, so the reader takes no
// lock.
//
// The variable fails closed. When it is set, a missing, unreadable, empty or
// malformed file is an error that names the variable. The CLI then does not
// fall back to MOBIUS_API_KEY or the saved profile, because for a coding agent
// those could be its owner's own credential.

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
)

// apiKeyFileEnv names the file that holds the API key.
const apiKeyFileEnv = "MOBIUS_API_KEY_FILE"

// maxAPIKeyFileBytes bounds one read of the key file. Mobius keys and tokens
// are well under 1 KiB; the bound keeps a path such as /dev/zero from making
// the CLI read forever.
const maxAPIKeyFileBytes = 64 << 10

// lookupAPIKeyFile returns the key file path from the environment, and
// whether the variable is set. A variable that is set to an empty value
// counts as set, so the caller fails closed rather than falling back.
func lookupAPIKeyFile() (string, bool) {
	return os.LookupEnv(apiKeyFileEnv)
}

// mobiusKeyPrefix matches the start of a Mobius key or token: mbx_, mba_,
// mbat_, mbc_, mbp_, mber_ and the like.
var mobiusKeyPrefix = regexp.MustCompile(`^mb[a-z]{1,4}_`)

// valueLooksLikeKey reports whether the variable's value is a key rather
// than a path: it starts like a Mobius key and has no path separator. It is
// easy to set MOBIUS_API_KEY_FILE where MOBIUS_API_KEY was meant, and then
// the value must not be echoed in an error or in `mobius auth status`, where
// it would reach a terminal, a CI log, or a coding agent's transcript. The
// check ignores surrounding whitespace, because a pasted key often carries a
// stray space or newline.
func valueLooksLikeKey(value string) bool {
	value = strings.TrimSpace(value)
	return mobiusKeyPrefix.MatchString(value) && !strings.ContainsAny(value, `/\`)
}

// errKeyFileHoldsKey is the error for a MOBIUS_API_KEY_FILE that holds a key.
// It does not echo the value.
var errKeyFileHoldsKey = fmt.Errorf("%s holds a key, not a file path. Put the key in MOBIUS_API_KEY instead", apiKeyFileEnv)

// keyFileForDisplay is the variable's value as `mobius auth status` shows it.
func keyFileForDisplay(path string) string {
	if valueLooksLikeKey(path) {
		return "hidden: the value looks like a key"
	}
	return path
}

// readAPIKeyFile reads the key from path and trims surrounding whitespace.
// Its errors name MOBIUS_API_KEY_FILE and the path but never the file's
// contents, and never a path that looks like a key.
func readAPIKeyFile(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%s is set but empty: set it to the path of a file that holds the API key, or unset it", apiKeyFileEnv)
	}
	if valueLooksLikeKey(path) {
		return "", errKeyFileHoldsKey
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", apiKeyFileEnv, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxAPIKeyFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s: read %s: %w", apiKeyFileEnv, path, err)
	}
	if len(data) > maxAPIKeyFileBytes {
		return "", fmt.Errorf("%s: %s is larger than %d bytes, so it does not hold an API key", apiKeyFileEnv, path, maxAPIKeyFileBytes)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("%s: %s is empty", apiKeyFileEnv, path)
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", fmt.Errorf("%s: %s must hold one API key with no spaces or line breaks in it", apiKeyFileEnv, path)
	}
	return key, nil
}

// apiKeyFileFunc adapts readAPIKeyFile to mobius.WithAPIKeyFunc, so the
// client reads the file again before each request.
func apiKeyFileFunc(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return readAPIKeyFile(path) }
}
