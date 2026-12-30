package mobius

import "strings"

func normalizeIdempotencyKey(value string) string {
	return strings.TrimSpace(value)
}
