package know

import (
	"regexp"
)

// tokenShape: the town's own tokens (every prefix pw<letter>_ it mints: session, runner, run,
// runner credential, registration), GitHub's, Anthropic's, an AWS key id, a JSON Web Token, a
// private key block, what follows "Bearer".
var tokenShape = regexp.MustCompile(`\bpw[a-z]_[A-Za-z0-9_-]{8,}|\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_[A-Za-z0-9_]{20,}|\bsk-ant-[A-Za-z0-9_-]{20,}|\bAKIA[0-9A-Z]{16}\b|\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----|(?i:\bbearer\s+)[A-Za-z0-9._~+/=-]{20,}`)

// Masked is s with anything shaped like a token replaced. It is what a prompt shows on the page,
// and what reaches knowledge: git never forgets, so a token an agent quoted never gets that far.
func Masked(s string) string {
	if !tokenShape.MatchString(s) {
		return s
	}
	return tokenShape.ReplaceAllString(s, "[masked: looks like a token]")
}

// maskAll is a field value with every string in it masked.
func maskAll(v any) any {
	switch x := v.(type) {
	case string:
		return Masked(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = maskAll(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = maskAll(e)
		}
		return out
	}
	return v
}

// maskPtr masks the string p points at.
func maskPtr(p *string) *string {
	if p == nil {
		return nil
	}
	s := Masked(*p)
	return &s
}
